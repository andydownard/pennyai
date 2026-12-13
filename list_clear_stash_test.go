package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
)

// LST-8: clearing the list stashes exactly what it deletes, and a repeat clear
// or a repeat undo can neither destroy the stash nor restore it twice.
// B-R2: a clear may carry the ids the user saw; the server then deletes only
// those, so an item a housemate added meanwhile survives. A clear with no ids
// keeps the old behaviour.

func w7Seed(t *testing.T, server *Server, userID, name string, checked bool) int64 {
	t.Helper()
	c := 0
	if checked {
		c = 1
	}
	res, err := server.db.Exec("INSERT INTO list_items (user_id, name, department, quantity, checked) VALUES (?, ?, 'Other', 1, ?)", userID, name, c)
	if err != nil {
		t.Fatalf("seed %s: %v", name, err)
	}
	id, _ := res.LastInsertId()
	return id
}

func w7Stash(t *testing.T, server *Server, userID string) []stashedItem {
	t.Helper()
	var raw string
	if err := server.db.QueryRow("SELECT COALESCE(last_cleared_items,'[]') FROM users WHERE id = ?", userID).Scan(&raw); err != nil {
		t.Fatalf("read stash: %v", err)
	}
	var out []stashedItem
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("stash is not JSON: %v (%q)", err, raw)
	}
	if out == nil && raw != "[]" {
		t.Fatalf("stash holds %q, want a JSON array", raw)
	}
	return out
}

func w7StashNames(t *testing.T, server *Server, userID string) []string {
	t.Helper()
	var names []string
	for _, s := range w7Stash(t, server, userID) {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	return names
}

func w7ListNames(t *testing.T, server *Server, userIDs ...string) []string {
	t.Helper()
	ph := strings.TrimSuffix(strings.Repeat("?,", len(userIDs)), ",")
	args := make([]interface{}, len(userIDs))
	for i, u := range userIDs {
		args[i] = u
	}
	rows, err := server.db.Query("SELECT name FROM list_items WHERE user_id IN ("+ph+") ORDER BY name", args...)
	if err != nil {
		t.Fatalf("list names: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func w7Clear(server *Server, all bool, body interface{}, cookie *http.Cookie) *httptest.ResponseRecorder {
	path := "/api/list/clear"
	if all {
		path += "?all=true"
	}
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	return doRequest(server.handleListClear, "POST", path, body, cookies)
}

func w7Restore(server *Server, cookie *http.Cookie) *httptest.ResponseRecorder {
	return doRequest(server.handleList, "POST", "/api/list/parse", map[string]string{"text": "undo that"}, []*http.Cookie{cookie})
}

func w7MockRestore(server *Server) {
	server.parseCommand = func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error) {
		return &ParsedCommand{Action: "restore", Message: "Restored your items!"}, nil
	}
}

func w7Eq(a, b []string) bool {
	return fmt.Sprint(a) == fmt.Sprint(b)
}

// --- LST-8 ---

func TestListClear_AllStashesUncheckedItemsToo(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070001")
	for _, n := range []string{"A", "B", "C"} {
		w7Seed(t, server, uid, n, true)
	}
	for _, n := range []string{"D", "E"} {
		w7Seed(t, server, uid, n, false)
	}

	if rr := w7Clear(server, true, nil, cookie); rr.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rr.Code, rr.Body.String())
	}
	if got := w7StashNames(t, server, uid); !w7Eq(got, []string{"A", "B", "C", "D", "E"}) {
		t.Fatalf("stash after clear-all = %v, want all five items", got)
	}
	if got := w7ListNames(t, server, uid); len(got) != 0 {
		t.Fatalf("list after clear-all = %v, want empty", got)
	}
}

func TestListClear_CheckedOnlyStashesAndDeletesOnlyChecked(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070002")
	w7Seed(t, server, uid, "Milk", true)
	w7Seed(t, server, uid, "Bread", false)

	if rr := w7Clear(server, false, nil, cookie); rr.Code != http.StatusOK {
		t.Fatalf("clear: %d", rr.Code)
	}
	if got := w7ListNames(t, server, uid); !w7Eq(got, []string{"Bread"}) {
		t.Fatalf("list = %v, want [Bread]", got)
	}
	if got := w7StashNames(t, server, uid); !w7Eq(got, []string{"Milk"}) {
		t.Fatalf("stash = %v, want [Milk]", got)
	}
}

func TestListClear_SecondClearKeepsStash(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070003")
	w7Seed(t, server, uid, "Milk", true)
	w7Seed(t, server, uid, "Eggs", true)

	if rr := w7Clear(server, false, nil, cookie); rr.Code != http.StatusOK {
		t.Fatalf("first clear: %d", rr.Code)
	}
	// Nothing left to delete: the stash must survive both kinds of repeat clear.
	if rr := w7Clear(server, false, nil, cookie); rr.Code != http.StatusOK {
		t.Fatalf("second clear: %d", rr.Code)
	}
	if rr := w7Clear(server, true, nil, cookie); rr.Code != http.StatusOK {
		t.Fatalf("third clear: %d", rr.Code)
	}
	if got := w7StashNames(t, server, uid); !w7Eq(got, []string{"Eggs", "Milk"}) {
		t.Fatalf("stash after repeat clears = %v, want [Eggs Milk]", got)
	}
}

func TestListClear_ThenRestoreReturnsEverything(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070004")
	for _, n := range []string{"A", "B", "C"} {
		w7Seed(t, server, uid, n, true)
	}
	w7Seed(t, server, uid, "D", false)
	w7Seed(t, server, uid, "E", false)

	w7Clear(server, true, nil, cookie)
	w7MockRestore(server)
	rr := w7Restore(server, cookie)
	if rr.Code != http.StatusCreated {
		t.Fatalf("restore: %d %s", rr.Code, rr.Body.String())
	}
	if got := w7ListNames(t, server, uid); !w7Eq(got, []string{"A", "B", "C", "D", "E"}) {
		t.Fatalf("list after undo = %v, want all five items back", got)
	}
	if got := w7Stash(t, server, uid); len(got) != 0 {
		t.Fatalf("stash after undo = %v, want empty", got)
	}
}

func TestRestore_RepeatUndoDoesNotDouble(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070005")
	w7Seed(t, server, uid, "Milk", true)
	w7Clear(server, false, nil, cookie)
	w7MockRestore(server)

	w7Restore(server, cookie)
	rr := w7Restore(server, cookie)
	var resp ParseResponse
	json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.Added != 0 {
		t.Fatalf("second undo added %d items, want 0", resp.Added)
	}
	if !strings.Contains(resp.Message, "anything to restore") {
		t.Fatalf("second undo message = %q", resp.Message)
	}
	if got := w7ListNames(t, server, uid); !w7Eq(got, []string{"Milk"}) {
		t.Fatalf("list = %v, want [Milk]", got)
	}
}

func TestRestore_NullStashIsNothingToRestore(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070006")
	// Rows written by the old code can hold JSON null.
	if _, err := server.db.Exec("UPDATE users SET last_cleared_items = 'null' WHERE id = ?", uid); err != nil {
		t.Fatal(err)
	}
	w7MockRestore(server)
	rr := w7Restore(server, cookie)
	if rr.Code != http.StatusCreated {
		t.Fatalf("restore: %d", rr.Code)
	}
	var resp ParseResponse
	json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.Added != 0 || !strings.Contains(resp.Message, "anything to restore") {
		t.Fatalf("resp = %+v", resp)
	}
}

func TestRestore_ConcurrentUndoDoesNotDouble(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070007")
	w7Seed(t, server, uid, "Milk", true)
	w7Seed(t, server, uid, "Eggs", true)
	w7Clear(server, false, nil, cookie)
	w7MockRestore(server)

	codes := make([]int, 8)
	added := make([]int, 8)
	hammer(t, 8, func(i int) {
		rr := w7Restore(server, cookie)
		codes[i] = rr.Code
		var resp ParseResponse
		json.Unmarshal(rr.Body.Bytes(), &resp)
		added[i] = resp.Added
	})
	total := 0
	for i := range codes {
		if codes[i] != http.StatusCreated {
			t.Errorf("request %d: status %d", i, codes[i])
		}
		total += added[i]
	}
	if total != 2 {
		t.Errorf("concurrent undos added %d items in all, want 2", total)
	}
	var rows int
	server.db.QueryRow("SELECT COUNT(*) FROM list_items WHERE user_id = ?", uid).Scan(&rows)
	var qty int
	server.db.QueryRow("SELECT COALESCE(SUM(quantity),0) FROM list_items WHERE user_id = ?", uid).Scan(&qty)
	if rows != 2 || qty != 2 {
		t.Errorf("after concurrent undo: %d rows, total quantity %d; want 2 and 2", rows, qty)
	}
}

func TestListClear_OtherHouseholdUntouched(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070008")
	_, other := loginUser(t, server, "5557070009")
	w7Seed(t, server, uid, "Mine", true)
	otherID := w7Seed(t, server, other, "Theirs", true)

	w7Clear(server, true, nil, cookie)
	// With ids, another household's id is ignored too.
	w7Seed(t, server, uid, "Mine2", true)
	w7Clear(server, true, map[string]interface{}{"ids": []int64{otherID}}, cookie)

	if got := w7ListNames(t, server, other); !w7Eq(got, []string{"Theirs"}) {
		t.Fatalf("other household's list = %v, want [Theirs]", got)
	}
	if got := w7Stash(t, server, other); len(got) != 0 {
		t.Fatalf("other user's stash = %v, want empty", got)
	}
	if got := w7ListNames(t, server, uid); !w7Eq(got, []string{"Mine2"}) {
		t.Fatalf("own list = %v, want [Mine2] (the ids named none of mine)", got)
	}
	if got := w7StashNames(t, server, uid); !w7Eq(got, []string{"Mine"}) {
		t.Fatalf("own stash = %v, want [Mine] (a clear that deleted nothing keeps it)", got)
	}
}

func TestListClear_Unauthenticated401(t *testing.T) {
	server := newTestServer(t)
	_, uid := loginUser(t, server, "5557070010")
	w7Seed(t, server, uid, "Milk", true)
	for _, all := range []bool{false, true} {
		if rr := w7Clear(server, all, map[string]interface{}{"ids": []int64{1}}, nil); rr.Code != http.StatusUnauthorized {
			t.Fatalf("all=%v: status %d, want 401", all, rr.Code)
		}
	}
	if got := w7ListNames(t, server, uid); !w7Eq(got, []string{"Milk"}) {
		t.Fatalf("list = %v", got)
	}
}

// --- B-R2: clear only the ids the user saw ---

func TestListClear_IDsKeepsItemAHousemateAddedMeanwhile(t *testing.T) {
	server := newTestServer(t)
	cookie, owner := loginUser(t, server, "5557070011")
	_, mate := loginUser(t, server, "5557070012")
	l26JoinHousehold(t, server, owner, mate)

	a := w7Seed(t, server, owner, "Milk", false)
	b := w7Seed(t, server, mate, "Eggs", true)
	// Penny asked "clear all 2 items?"; meanwhile the housemate adds Bread.
	w7Seed(t, server, mate, "Bread", false)

	rr := w7Clear(server, true, map[string]interface{}{"ids": []int64{a, b}}, cookie)
	if rr.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rr.Code, rr.Body.String())
	}
	if got := w7ListNames(t, server, owner, mate); !w7Eq(got, []string{"Bread"}) {
		t.Fatalf("household list = %v, want [Bread]", got)
	}
	if got := w7StashNames(t, server, owner); !w7Eq(got, []string{"Eggs", "Milk"}) {
		t.Fatalf("stash = %v, want [Eggs Milk]", got)
	}
	if body := parseJSON(rr); body["success"] != true {
		t.Fatalf("body = %v, want success:true", body)
	}
}

func TestListClear_IDsCheckedModeSkipsItemsUncheckedMeanwhile(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070013")
	a := w7Seed(t, server, uid, "Milk", true)
	b := w7Seed(t, server, uid, "Eggs", true)
	// Someone unchecks Eggs after Penny counted it, and checks a new item.
	server.db.Exec("UPDATE list_items SET checked = 0 WHERE id = ?", b)
	w7Seed(t, server, uid, "Jam", true)

	w7Clear(server, false, map[string]interface{}{"ids": []int64{a, b}}, cookie)
	if got := w7ListNames(t, server, uid); !w7Eq(got, []string{"Eggs", "Jam"}) {
		t.Fatalf("list = %v, want [Eggs Jam]", got)
	}
	if got := w7StashNames(t, server, uid); !w7Eq(got, []string{"Milk"}) {
		t.Fatalf("stash = %v, want [Milk]", got)
	}
}

func TestListClear_NoIDsKeepsLegacyClearAll(t *testing.T) {
	// Backward compatibility: an old client sends no body and clears everything.
	server := newTestServer(t)
	cookie, owner := loginUser(t, server, "5557070014")
	_, mate := loginUser(t, server, "5557070015")
	l26JoinHousehold(t, server, owner, mate)
	w7Seed(t, server, owner, "Milk", false)
	w7Seed(t, server, mate, "Bread", false)

	if rr := w7Clear(server, true, nil, cookie); rr.Code != http.StatusOK {
		t.Fatalf("clear: %d", rr.Code)
	}
	if got := w7ListNames(t, server, owner, mate); len(got) != 0 {
		t.Fatalf("list = %v, want empty", got)
	}
	// An empty JSON object is the same as no body.
	w7Seed(t, server, mate, "Jam", false)
	if rr := w7Clear(server, true, map[string]interface{}{}, cookie); rr.Code != http.StatusOK {
		t.Fatalf("clear {}: %d", rr.Code)
	}
	if got := w7ListNames(t, server, owner, mate); len(got) != 0 {
		t.Fatalf("list after {} = %v, want empty", got)
	}
}

func TestListClear_EmptyIDsDeletesNothing(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070016")
	w7Seed(t, server, uid, "Milk", true)
	if rr := w7Clear(server, true, map[string]interface{}{"ids": []int64{}}, cookie); rr.Code != http.StatusOK {
		t.Fatalf("clear: %d", rr.Code)
	}
	if got := w7ListNames(t, server, uid); !w7Eq(got, []string{"Milk"}) {
		t.Fatalf("list = %v, want [Milk]", got)
	}
}

func TestListClear_MalformedBody400(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070017")
	w7Seed(t, server, uid, "Milk", true)
	for _, body := range []string{`{"ids":"x"}`, `{"ids":[1,`, `[1,2]`} {
		req := httptest.NewRequest("POST", "/api/list/clear?all=true", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		server.handleListClear(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("body %s: status %d, want 400", body, rr.Code)
		}
	}
	if got := w7ListNames(t, server, uid); !w7Eq(got, []string{"Milk"}) {
		t.Fatalf("list = %v, want [Milk]: a bad request must delete nothing", got)
	}
}

func TestListClear_TooManyIDs400(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070018")
	w7Seed(t, server, uid, "Milk", true)
	ids := make([]int64, maxClearIDs+1)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	if rr := w7Clear(server, true, map[string]interface{}{"ids": ids}, cookie); rr.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rr.Code)
	}
}

func TestListClear_RepeatWithSameIDsIsIdempotent(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070019")
	a := w7Seed(t, server, uid, "Milk", true)
	b := w7Seed(t, server, uid, "Eggs", false)
	body := map[string]interface{}{"ids": []int64{a, b}}
	w7Clear(server, true, body, cookie)
	if rr := w7Clear(server, true, body, cookie); rr.Code != http.StatusOK {
		t.Fatalf("repeat: %d", rr.Code)
	}
	if got := w7StashNames(t, server, uid); !w7Eq(got, []string{"Eggs", "Milk"}) {
		t.Fatalf("stash after repeat = %v", got)
	}
}

func TestListClear_RateLimited(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5557070020")
	for i := 0; i < clearsPerHour; i++ {
		if rr := w7Clear(server, false, nil, cookie); rr.Code != http.StatusOK {
			t.Fatalf("clear %d: %d", i, rr.Code)
		}
	}
	if rr := w7Clear(server, false, nil, cookie); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("clear past the limit: %d, want 429", rr.Code)
	}
}

// Two household members clear at once: each item is deleted, and stashed, by
// exactly one of them; then both undo at once and each item comes back once.
func TestListClear_HouseholdConcurrentClearAndUndo(t *testing.T) {
	server := newTestServer(t)
	c1, owner := loginUser(t, server, "5557070021")
	c2, mate := loginUser(t, server, "5557070022")
	l26JoinHousehold(t, server, owner, mate)
	var want []string
	for i := 0; i < 20; i++ {
		n := fmt.Sprintf("item%02d", i)
		uid := owner
		if i%2 == 1 {
			uid = mate
		}
		w7Seed(t, server, uid, n, i%3 != 0)
		want = append(want, n)
	}
	sort.Strings(want)

	cookies := []*http.Cookie{c1, c2}
	hammer(t, 2, func(i int) {
		if rr := w7Clear(server, true, nil, cookies[i]); rr.Code != http.StatusOK {
			t.Errorf("clear %d: %d %s", i, rr.Code, rr.Body.String())
		}
	})
	stashed := append(w7StashNames(t, server, owner), w7StashNames(t, server, mate)...)
	sort.Strings(stashed)
	if !w7Eq(stashed, want) {
		t.Fatalf("union of stashes = %v, want each item exactly once: %v", stashed, want)
	}

	w7MockRestore(server)
	hammer(t, 4, func(i int) {
		w7Restore(server, cookies[i%2])
	})
	if got := w7ListNames(t, server, owner, mate); !w7Eq(got, want) {
		t.Fatalf("list after concurrent undo = %v, want each item once", got)
	}
	var qty int
	server.db.QueryRow("SELECT COALESCE(SUM(quantity),0) FROM list_items WHERE user_id IN (?, ?)", owner, mate).Scan(&qty)
	if qty != len(want) {
		t.Fatalf("total quantity %d, want %d", qty, len(want))
	}
}

// w7FailInsertsNamed makes every INSERT of a list item with this name fail.
func w7FailInsertsNamed(t *testing.T, server *Server, name string) {
	t.Helper()
	if _, err := server.db.Exec(`CREATE OR REPLACE FUNCTION w7_fail_insert() RETURNS trigger AS $f$
BEGIN
  IF NEW.name = '` + name + `' THEN RAISE EXCEPTION 'w7 forced failure'; END IF;
  RETURN NEW;
END $f$ LANGUAGE plpgsql`); err != nil {
		t.Fatalf("create function: %v", err)
	}
	if _, err := server.db.Exec("CREATE TRIGGER w7_fail_insert BEFORE INSERT ON list_items FOR EACH ROW EXECUTE FUNCTION w7_fail_insert()"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
}

// Release review #8: the restore and the emptying of the stash commit in one
// transaction. When any item cannot be restored, nothing is restored and the
// whole stash stays, so an interrupted undo can never lose items.
func TestRestore_FailedInsertRestoresNothingAndKeepsWholeStash(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070023")
	w7Seed(t, server, uid, "Milk", true)
	w7Seed(t, server, uid, "Boom", true)
	w7Clear(server, false, nil, cookie)
	w7FailInsertsNamed(t, server, "Boom")
	w7MockRestore(server)

	rr := w7Restore(server, cookie)
	var resp ParseResponse
	json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.Added != 0 || resp.Message != parseFailedMessage {
		t.Fatalf("resp = added %d, message %q; want 0 and the failure message", resp.Added, resp.Message)
	}
	if got := w7ListNames(t, server, uid); len(got) != 0 {
		t.Fatalf("list = %v, want empty: a partial restore must roll back", got)
	}
	if got := w7StashNames(t, server, uid); !w7Eq(got, []string{"Boom", "Milk"}) {
		t.Fatalf("stash = %v, want [Boom Milk]: every item must stay undoable", got)
	}

	// Once the cause is gone, the same undo restores everything.
	if _, err := server.db.Exec("DROP TRIGGER w7_fail_insert ON list_items"); err != nil {
		t.Fatal(err)
	}
	rr = w7Restore(server, cookie)
	resp = ParseResponse{}
	json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.Added != 2 {
		t.Fatalf("retry added %d, want 2", resp.Added)
	}
	if got := w7StashNames(t, server, uid); len(got) != 0 {
		t.Fatalf("stash after a full restore = %v, want empty", got)
	}
}

func TestRestore_EverythingFailsKeepsStashAndSaysListUnchanged(t *testing.T) {
	server := newTestServer(t)
	cookie, uid := loginUser(t, server, "5557070024")
	w7Seed(t, server, uid, "Boom", true)
	w7Clear(server, false, nil, cookie)
	w7FailInsertsNamed(t, server, "Boom")
	w7MockRestore(server)

	rr := w7Restore(server, cookie)
	var resp ParseResponse
	json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.Added != 0 || resp.Message != parseFailedMessage {
		t.Fatalf("resp = added %d, message %q", resp.Added, resp.Message)
	}
	if got := w7StashNames(t, server, uid); !w7Eq(got, []string{"Boom"}) {
		t.Fatalf("stash = %v, want [Boom]", got)
	}
}

func TestListClear_LimitDoesNotBlockParse(t *testing.T) {
	server := newTestServer(t)
	cookie, _ := loginUser(t, server, "5557070026")
	for i := 0; i < clearsPerHour; i++ {
		w7Clear(server, false, nil, cookie)
	}
	if rr := doRequest(server.handleList, "POST", "/api/list/parse", map[string]string{"text": "milk"}, []*http.Cookie{cookie}); rr.Code == http.StatusTooManyRequests {
		t.Fatalf("parse after %d clears: 429; the clear and parse limits must be separate", clearsPerHour)
	}
}
